package relay

import (
	"bytes"
	"fmt"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
)

// PrepareResponsesRequest applies the same model, conversion and channel rules
// for HTTP and WebSocket requests. The caller closes closer after the attempt;
// passthrough bodies remain owned by the incoming request's BodyStorage.
// The returned adaptor retains route/conversion state for DoRequest/DoResponse.
func PrepareResponsesRequest(c *gin.Context, info *relaycommon.RelayInfo, req *dto.OpenAIResponsesRequest) (relaychannel.Adaptor, common.ReplayableBody, io.Closer, *types.NewAPIError) {
	info.InitChannelMeta(c)
	if info.RelayMode == relayconstant.RelayModeResponsesCompact &&
		!common.SupportsResponsesCompact(info.ChannelType, info.ApiType) {
		return nil, nil, nil, types.NewErrorWithStatusCode(
			fmt.Errorf("unsupported endpoint %q for api type %d", "/v1/responses/compact", info.ApiType),
			types.ErrorCodeInvalidRequest,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}

	var request *dto.OpenAIResponsesRequest
	var err error
	largeNative := info.ChannelType == constant.ChannelTypeOpenAI && len(req.Input) > 16<<20 && req.ReasoningConversion == nil
	if largeNative {
		copyRequest := *req
		if req.Reasoning != nil {
			reasoningCopy := *req.Reasoning
			copyRequest.Reasoning = &reasoningCopy
		}
		request = &copyRequest
	} else {
		request, err = common.DeepCopy(req)
	}
	if err != nil {
		return nil, nil, nil, types.NewError(fmt.Errorf("failed to copy responses request: %w", err), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	if err := helper.ModelMappedHelper(c, info, request); err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
	}
	if err := helper.ApplyReasoningModelSuffix(c, info, request); err != nil {
		return nil, nil, nil, newConvertRequestFailedError(c, info, err)
	}

	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return nil, nil, nil, types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		if _, err := relaycommon.ApplyHeaderOnlyOverride(info); err != nil {
			return nil, nil, nil, newAPIErrorFromParamOverride(err)
		}
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return nil, nil, nil, types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
		}
		body := common.NewReplayableBodyReader(storage)
		return adaptor, body, io.NopCloser(body), nil
	}

	convertedRequest, err := adaptor.ConvertOpenAIResponsesRequest(c, info, *request)
	if err != nil {
		return nil, nil, nil, newConvertRequestFailedError(c, info, err)
	}
	relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)
	if largeNative {
		if native, ok := convertedRequest.(dto.OpenAIResponsesRequest); ok {
			if headerOnly, headerErr := relaycommon.ApplyHeaderOnlyOverride(info); headerErr != nil {
				return nil, nil, nil, newAPIErrorFromParamOverride(headerErr)
			} else if headerOnly {
				input := native.Input
				native.Input = nil
				meta, encodeErr := common.Marshal(native)
				if encodeErr == nil {
					meta, encodeErr = relaycommon.RemoveDisabledFields(meta, info.ChannelOtherSettings, false)
				}
				if encodeErr != nil {
					return nil, nil, nil, types.NewError(encodeErr, types.ErrorCodeConvertRequestFailed)
				}
				writer := common.NewBodySpoolWriter(c.Request.Context(), int64(len(meta)+len(input)+32))
				defer writer.Close()
				_, encodeErr = writer.Write(bytes.TrimSuffix(meta, []byte("}")))
				if encodeErr == nil {
					_, encodeErr = writer.Write([]byte(",\"input\":"))
				}
				if encodeErr == nil {
					_, encodeErr = writer.Write(input)
				}
				if encodeErr == nil {
					_, encodeErr = writer.Write([]byte("}"))
				}
				if encodeErr != nil {
					return nil, nil, nil, types.NewError(encodeErr, types.ErrorCodeConvertRequestFailed)
				}
				storage, encodeErr := writer.Finish()
				if encodeErr != nil {
					return nil, nil, nil, types.NewError(encodeErr, types.ErrorCodeConvertRequestFailed)
				}
				return adaptor, common.NewReplayableBodyReader(storage), storage, nil
			}
		}
	}
	jsonData, err := common.Marshal(convertedRequest)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	if len(info.ParamOverride) > 0 {
		jsonData, err = relaycommon.ApplyParamOverrideWithRelayInfo(jsonData, info)
		if err != nil {
			return nil, nil, nil, newAPIErrorFromParamOverride(err)
		}
	}

	logger.LogDebug(c, "requestBody: %s", jsonData)
	body, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	return adaptor, body, closer, nil
}
